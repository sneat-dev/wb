package gitwrite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/checkoutmarker"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/hostload"
	"github.com/sneat-dev/wb/internal/landinglane"
	"github.com/sneat-dev/wb/internal/locallink"
	"github.com/sneat-dev/wb/internal/process"
	"github.com/sneat-dev/wb/internal/provenance"
	"github.com/sneat-dev/wb/internal/runlog"
	"github.com/sneat-dev/wb/internal/runqueue"
	"github.com/sneat-dev/wb/internal/streams"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktrees"
)

const (
	ResultSchemaVersion = 1

	RefusalCanonicalClone        = "canonical_clone"
	RefusalDefaultBranch         = "default_branch"
	RefusalProtectedBranch       = "protected_branch"
	RefusalNoVerifyDisallowed    = "no_verify_disallowed"
	RefusalForceReasonRequired   = "force_push_reason_required"
	RefusalLiveLocalLink         = "live_local_link"
	RefusalLaneConflict          = "lane_conflict"
	RefusalBranchClaimedByLane   = "branch_claimed_by_merge_lane"
	RefusalReceiptOutOfSync      = "receipt_out_of_sync"
	RefusalNonFastForward        = "non_fast_forward_candidate"
	RefusalPreflightFailed       = "preflight_failed"
	RefusalHookFailed            = "hook_failed"
	RefusalHostSaturated         = "host_saturated"
	RefusalNothingToCommit       = "nothing_to_commit"
	RefusalDetachedHead          = "detached_head"
	RefusalInvalidInput          = "invalid_input"
	RefusalCIWaitIncomplete      = "ci_wait_incomplete"
	RefusalWorktreeMarkerUnknown = "checkout_unrecognized"
)

// RefusalError is a structured, actionable refusal returned by `wb git commit`
// or `wb git push`. Usage=true maps to CLI exit code 2; Usage=false maps to
// findings exit code 1.
type RefusalError struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
	Remedy string `json:"remedy,omitempty"`
	Usage  bool   `json:"-"`
}

func (e *RefusalError) Error() string {
	if e.Remedy != "" {
		return fmt.Sprintf("%s (%s)", e.Reason, e.Remedy)
	}
	return e.Reason
}

// MergeLaneClaimView mirrors orchestrate.MergeLaneClaim without creating a
// package cycle between internal/gitwrite and internal/orchestrate.
type MergeLaneClaimView struct {
	Lane        string
	Target      string
	Status      string
	ReceiptPath string
}

// IntegrationReceiptView mirrors orchestrate.IntegrationReceiptMatch.
type IntegrationReceiptView struct {
	ReceiptPath           string
	ReceiptID             string
	Lane                  string
	Target                string
	Branch                string
	CandidateSHA          string
	PublishedCandidateSHA string
	PullRequest           string
	Status                string
	LaneOwner             *landinglane.Record
}

// OpenPullRequestView holds corroborating PR metadata for `wb git push --wait`.
type OpenPullRequestView struct {
	Number     int
	URL        string
	BaseBranch string
}

// CommandResult captures output and exit status from an external subprocess.
type CommandResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	UserCPU   time.Duration
	SystemCPU time.Duration
}

// CommandRunner executes a command in dir with optional extra env vars and stdin.
type CommandRunner func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error)

// AdmissionFunc acquires CPU admission for a governed hook or preflight command.
type AdmissionFunc func(ctx context.Context, projectsRoot string, units int, self runqueue.Participant) (runqueue.Admission, error)

// Dependencies supplies all side-effecting seams so Service is fully unit-testable.
type Dependencies struct {
	Now                    func() time.Time
	RunCommand             CommandRunner
	DescribeCheckout       func(path string, opts checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error)
	ReadManifest           func(worktree string) (worktrees.Manifest, error)
	CurrentSessionIdentity func() worktrees.AgentIdentity
	UmbrellaForWorktree    func(projectsRoot, worktree string) string
	ResolvePolicy          func(configPath, repoRoot, repository string) (wbconfig.ResolvedGitPolicy, error)
	ResolveLoadFloor       func(configPath string) (float64, string)
	CheckHostLoad          func(reader hostload.Reader, floor float64, override bool) error
	HostLoadReader         hostload.Reader
	AdmitCPU               AdmissionFunc
	CheckLiveLinks         func(projectsRoot, worktree string) ([]locallink.LiveLink, error)
	ReadLandingLane        func(wbHome, repository, target string) (landinglane.Record, bool, error)
	ActiveMergeLaneClaim   func(projectsRoot, repository, branch string) (*MergeLaneClaimView, error)
	FindIntegrationReceipt func(projectsRoot, repository, branch string) (*IntegrationReceiptView, error)
	SyncIntegrationReceipt func(receiptPath, expectedPreviousSHA, newSHA string, now time.Time) error
	LookupOpenPullRequest  func(ctx context.Context, dir, repository, branch string) (*OpenPullRequestView, error)
	WaitChecks             func(ctx context.Context, opts githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error)
	BeginRunLog            func(cwd string, argv []string, now time.Time) (runlog.Recorder, error)
	AppendTelemetry        func(projectsRoot string, event TelemetryEvent) error
	WriteTempFile          func(pattern string, data []byte) (string, error)
	PID                    func() int
}

// Service implements governed `wb git commit` and `wb git push`.
type Service struct {
	deps Dependencies
}

// NewService constructs a Service with production defaults for any nil dependency.
func NewService(deps Dependencies) *Service {
	if deps.Now == nil {
		deps.Now = func() time.Time { return time.Now().UTC() }
	}
	if deps.RunCommand == nil {
		deps.RunCommand = defaultCommandRunner
	}
	if deps.DescribeCheckout == nil {
		deps.DescribeCheckout = checkoutmarker.Describe
	}
	if deps.ReadManifest == nil {
		deps.ReadManifest = worktrees.ReadManifest
	}
	if deps.CurrentSessionIdentity == nil {
		deps.CurrentSessionIdentity = worktrees.CurrentIdentity
	}
	if deps.UmbrellaForWorktree == nil {
		deps.UmbrellaForWorktree = worktrees.UmbrellaForWorktree
	}
	if deps.ResolvePolicy == nil {
		deps.ResolvePolicy = wbconfig.ResolveGitPolicy
	}
	if deps.ResolveLoadFloor == nil {
		deps.ResolveLoadFloor = hostload.Resolve
	}
	if deps.CheckHostLoad == nil {
		deps.CheckHostLoad = hostload.Check
	}
	if deps.HostLoadReader == nil {
		deps.HostLoadReader = hostload.System
	}
	if deps.AdmitCPU == nil {
		deps.AdmitCPU = runqueue.AdmitExplicit
	}
	if deps.CheckLiveLinks == nil {
		deps.CheckLiveLinks = defaultCheckLiveLinks
	}
	if deps.ReadLandingLane == nil {
		deps.ReadLandingLane = landinglane.Read
	}
	if deps.LookupOpenPullRequest == nil {
		run := deps.RunCommand
		deps.LookupOpenPullRequest = func(ctx context.Context, dir, repository, branch string) (*OpenPullRequestView, error) {
			return lookupOpenPullRequestWithRunner(ctx, run, dir, repository, branch)
		}
	}
	if deps.WaitChecks == nil {
		deps.WaitChecks = githubchecks.WaitForCommitChecks
	}
	if deps.BeginRunLog == nil {
		deps.BeginRunLog = runlog.Begin
	}
	if deps.AppendTelemetry == nil {
		deps.AppendTelemetry = defaultAppendTelemetry
	}
	if deps.WriteTempFile == nil {
		deps.WriteTempFile = writePrivateTempFile
	}
	if deps.PID == nil {
		deps.PID = os.Getpid
	}
	return &Service{deps: deps}
}

func defaultCommandRunner(ctx context.Context, dir string, extraEnv []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
	// Interactive keeps git in the caller's foreground process group, so a
	// hook, credential helper or signing prompt that reads the terminal still
	// can; it is the same exec.CommandContext command as before.
	cmd := process.CommandContextInteractive(ctx, true, name, args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	env := console.Env()
	if len(extraEnv) > 0 {
		env = append(env, extraEnv...)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := CommandResult{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if cmd.ProcessState != nil {
		res.UserCPU = cmd.ProcessState.UserTime()
		res.SystemCPU = cmd.ProcessState.SystemTime()
	}
	if err != nil {
		res.ExitCode = 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		}
		return res, err
	}
	return res, nil
}

func defaultCheckLiveLinks(projectsRoot, worktree string) ([]locallink.LiveLink, error) {
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return nil, err
	}
	store := streams.OpenAt(filepath.Join(home, "streams"))
	return locallink.HasLiveLink(store, worktree)
}

func defaultAppendTelemetry(projectsRoot string, event TelemetryEvent) error {
	path, err := TelemetryPath(projectsRoot)
	if err != nil {
		return err
	}
	return AppendTelemetry(path, event)
}

type checkoutInfo struct {
	WorkDir       string
	RepoRoot      string
	Kind          checkoutmarker.Kind
	Repository    string
	Branch        string
	DefaultBranch string
	BaseBranch    string
	Manifest      worktrees.Manifest
	HasManifest   bool
}

func (s *Service) inspectCheckout(ctx context.Context, workDir, projectsRoot string) (checkoutInfo, error) {
	if strings.TrimSpace(workDir) == "" {
		wd, _ := os.Getwd()
		workDir = wd
	}
	absDir, _ := filepath.Abs(workDir)

	topRes, err := s.deps.RunCommand(ctx, absDir, nil, nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return checkoutInfo{}, &RefusalError{
			Code:   RefusalWorktreeMarkerUnknown,
			Reason: fmt.Sprintf("%s is not inside a Git repository", absDir),
			Remedy: "run inside a WB worktree created with `wb worktree create`",
		}
	}
	repoRoot := strings.TrimSpace(topRes.Stdout)

	info := checkoutInfo{
		WorkDir:  absDir,
		RepoRoot: repoRoot,
	}

	if insp, descErr := s.deps.DescribeCheckout(repoRoot, checkoutmarker.DescribeOptions{ProjectsRoot: projectsRoot}); descErr == nil {
		info.Kind = insp.Descriptor.Kind
		info.Repository = strings.TrimSpace(insp.Descriptor.Repository)
		info.BaseBranch = strings.TrimSpace(insp.Descriptor.BaseBranch)
	}

	if manifest, mErr := s.deps.ReadManifest(repoRoot); mErr == nil {
		info.Manifest = manifest
		info.HasManifest = true
		if info.Repository == "" {
			info.Repository = strings.TrimSpace(manifest.Repository)
		}
		if info.BaseBranch == "" {
			info.BaseBranch = strings.TrimSpace(manifest.Base)
		}
	}

	if info.Repository == "" {
		if urlRes, uErr := s.deps.RunCommand(ctx, repoRoot, nil, nil, "git", "remote", "get-url", "origin"); uErr == nil {
			info.Repository = parseRepoSlugFromURL(strings.TrimSpace(urlRes.Stdout))
		}
	}

	branchRes, err := s.deps.RunCommand(ctx, repoRoot, nil, nil, "git", "branch", "--show-current")
	if err != nil {
		return checkoutInfo{}, fmt.Errorf("inspect current branch: %w", err)
	}
	info.Branch = strings.TrimSpace(branchRes.Stdout)

	// Resolve default branch locally from origin/HEAD without network I/O.
	if symRes, sErr := s.deps.RunCommand(ctx, repoRoot, nil, nil, "git", "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); sErr == nil {
		trimmed := strings.TrimSpace(symRes.Stdout)
		info.DefaultBranch = strings.TrimPrefix(trimmed, "origin/")
	}
	if info.BaseBranch == "" {
		info.BaseBranch = info.DefaultBranch
	}
	if info.BaseBranch == "" {
		info.BaseBranch = "main"
	}

	return info, nil
}

func isProtectedBranch(branch, defaultBranch string) bool {
	b := strings.TrimSpace(branch)
	if b == "" {
		return false
	}
	if b == "main" || b == "master" {
		return true
	}
	return defaultBranch != "" && b == strings.TrimSpace(defaultBranch)
}

func isSharedOrIntegrationBranch(branch string) bool {
	b := strings.TrimSpace(branch)
	return strings.HasPrefix(b, "wb/integration/") || strings.HasPrefix(b, "stream/")
}

func parseRepoSlugFromURL(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(raw, ".git")
	if raw == "" {
		return ""
	}
	// HTTPS or file URL
	if idx := strings.Index(raw, "://"); idx >= 0 {
		rest := raw[idx+3:]
		if slash := strings.Index(rest, "/"); slash >= 0 {
			return lastTwoSegments(rest[slash+1:])
		}
		return ""
	}
	// SSH scp-like syntax: git@github.com:owner/repo
	if idx := strings.Index(raw, ":"); idx > 0 && !strings.Contains(raw[:idx], "/") {
		path := strings.TrimPrefix(raw[idx+1:], "/")
		return lastTwoSegments(path)
	}
	return ""
}

func lastTwoSegments(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

var gitTrailerLinePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*: .+$`)

func appendGitTrailer(message, key, value string) string {
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if key == "" || value == "" {
		return message
	}
	trailer := key + ": " + value
	normalized := strings.ReplaceAll(message, "\r\n", "\n")
	trimmedRight := strings.TrimRight(normalized, "\n")
	for _, line := range strings.Split(trimmedRight, "\n") {
		if strings.EqualFold(strings.TrimSpace(line), trailer) {
			return message
		}
	}
	if strings.TrimSpace(trimmedRight) == "" {
		return trailer
	}
	if endsWithGitTrailerBlock(trimmedRight) {
		return trimmedRight + "\n" + trailer
	}
	return trimmedRight + "\n\n" + trailer
}

func endsWithGitTrailerBlock(message string) bool {
	paragraphs := strings.Split(message, "\n\n")
	if len(paragraphs) < 2 {
		return false
	}
	last := strings.Split(paragraphs[len(paragraphs)-1], "\n")
	for _, line := range last {
		if !gitTrailerLinePattern.MatchString(line) {
			return false
		}
	}
	return true
}

type hookExecutionOutcome struct {
	Ran        bool
	Passed     bool
	DurationMS int64
	QueueWait  time.Duration
	CPUUnits   int
	Output     string
}

func (s *Service) runGovernedHook(
	ctx context.Context,
	repoRoot, projectsRoot, configPath, hookName string,
	units int,
	extraEnv []string,
	stdin io.Reader,
	hookArgs ...string,
) (hookExecutionOutcome, error) {
	// Check host load floor before acquiring CPU admission.
	floor, _ := s.deps.ResolveLoadFloor(configPath)
	if err := s.deps.CheckHostLoad(s.deps.HostLoadReader, floor, false); err != nil {
		return hookExecutionOutcome{}, &RefusalError{
			Code:   RefusalHostSaturated,
			Reason: fmt.Sprintf("host is too saturated to run %s hook: %v", hookName, err),
			Remedy: "wait for host load to drop or check `wb run --queue`",
		}
	}

	admission, err := s.deps.AdmitCPU(ctx, projectsRoot, units, runqueue.Participant{
		PID:      s.deps.PID(),
		Summary:  "wb git " + hookName,
		Worktree: repoRoot,
	})
	if err != nil {
		return hookExecutionOutcome{}, fmt.Errorf("acquire CPU admission for %s hook: %w", hookName, err)
	}
	defer admission.Lease.Release()

	env := append([]string(nil), extraEnv...)
	if admission.Units > 0 {
		env = append(env, "GOMAXPROCS="+runqueue.GovernGOMAXPROCS(os.Getenv("GOMAXPROCS"), admission.Units))
	}

	started := s.deps.Now()
	args := []string{"hook", "run", "--ignore-missing"}
	if stdin != nil {
		payload, err := io.ReadAll(stdin)
		if err != nil {
			return hookExecutionOutcome{}, fmt.Errorf("read %s hook stdin: %w", hookName, err)
		}
		tmpStdinPath, tmpErr := s.deps.WriteTempFile("wb-git-hook-stdin-*", payload)
		if tmpErr != nil {
			return hookExecutionOutcome{}, fmt.Errorf("create %s hook stdin file: %w", hookName, tmpErr)
		}
		defer func() { _ = os.Remove(tmpStdinPath) }()
		args = append(args, "--to-stdin", tmpStdinPath)
	}
	args = append(args, hookName)
	if len(hookArgs) > 0 {
		args = append(args, "--")
		args = append(args, hookArgs...)
	}

	res, runErr := s.deps.RunCommand(ctx, repoRoot, env, nil, "git", args...)
	dur := nonNegMS(s.deps.Now().Sub(started).Milliseconds())
	combined := strings.TrimSpace(strings.TrimSpace(res.Stdout) + "\n" + strings.TrimSpace(res.Stderr))
	outcome := hookExecutionOutcome{
		Ran:        true,
		Passed:     runErr == nil,
		DurationMS: dur,
		QueueWait:  admission.Waited,
		CPUUnits:   admission.Units,
		Output:     combined,
	}
	if runErr != nil {
		return outcome, &RefusalError{
			Code:   RefusalHookFailed,
			Reason: fmt.Sprintf("%s hook failed: %s", hookName, firstNonEmpty(combined, runErr.Error())),
			Remedy: "fix the reported hook failure and retry",
		}
	}
	return outcome, nil
}

type actorProvenance struct {
	SessionID        string
	HarnessSessionID string
	Harness          string
	Model            string
	AgentID          string
	EffortID         string
	Task             string
	RunID            string
}

func (s *Service) resolveActorProvenance(info checkoutInfo) actorProvenance {
	envProv := provenance.FromEnv()
	ident := s.deps.CurrentSessionIdentity()
	p := actorProvenance{
		SessionID:        strings.TrimSpace(ident.WBSessionID),
		HarnessSessionID: envProv.HarnessSessionID,
		Harness:          firstNonEmpty(strings.TrimSpace(ident.Runtime), envProv.Harness),
		Model:            strings.TrimSpace(ident.Model),
		AgentID:          firstNonEmpty(strings.TrimSpace(ident.AgentID), envProv.AgentID),
	}
	if info.HasManifest {
		p.EffortID = strings.TrimSpace(info.Manifest.EffortID)
		p.Task = strings.TrimSpace(info.Manifest.EffortID)
		p.RunID = strings.TrimSpace(info.Manifest.RunID)
		if p.Model == "" {
			p.Model = strings.TrimSpace(info.Manifest.Model)
		}
		if p.Harness == "" {
			p.Harness = strings.TrimSpace(info.Manifest.AgentRuntime)
		}
		if p.AgentID == "" {
			p.AgentID = strings.TrimSpace(info.Manifest.AgentID)
		}
	}
	if p.SessionID == "" {
		p.SessionID = p.HarnessSessionID
	}
	return p
}

func writePrivateTempFile(pattern string, data []byte) (string, error) {
	return writePrivateTempFileIn("", pattern, data)
}

// writePrivateTempFileIn reserves a 0600 scratch file holding data. Only the
// reservation can fail: a write or close failure leaves the name in place and
// is not reported, exactly as before the move onto filewrite.CreateScratch.
func writePrivateTempFileIn(dir, pattern string, data []byte) (string, error) {
	name, err := filewrite.CreateScratch(dir, pattern, 0, data, nil)
	if name == "" {
		return "", err
	}
	return name, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
