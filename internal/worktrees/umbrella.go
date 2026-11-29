package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreeproof"
)

const effortUmbrellaFileName = "umbrella.json"

// EffortUmbrella is the single authoritative umbrella attachment stored at
// <home>/worklogs/<effort>/umbrella.json.
type EffortUmbrella struct {
	Version int       `json:"version"`
	Ref     string    `json:"ref"`
	SetAt   time.Time `json:"set_at"`
	SetBy   string    `json:"set_by,omitempty"`
}

// SetUmbrellaResult summarizes attaching an umbrella reference to a task.
type SetUmbrellaResult struct {
	Task         string   `json:"task"`
	Umbrella     string   `json:"umbrella"`
	Claims       int      `json:"claims"`
	Repositories []string `json:"repositories"`
}

// ResolveUmbrellaDefaultRegistry resolves the default umbrella registry by
// layering user/fleet config (~/.config/wb/worktrees.yaml) and any optional
// repository configs (<repoPath>/.wb/worktrees.yaml). Repository configuration
// overrides fleet configuration; conflicting repository defaults are refused.
func ResolveUmbrellaDefaultRegistry(repoPaths ...string) (string, error) {
	return resolveUmbrellaDefaultRegistry(configuredUserWorktreesConfig, repoPaths...)
}

func resolveUmbrellaDefaultRegistry(loadUser func() (branchConfigFile, bool, string, error), repoPaths ...string) (string, error) {
	registry := umbrella.DefaultRegistry
	userCfg, found, _, err := loadUser()
	if err != nil {
		return "", err
	}
	if found && userCfg.Umbrella.DefaultRegistry != nil {
		registry = *userCfg.Umbrella.DefaultRegistry
	}
	var repoRegistry, repoSource string
	for _, repoPath := range repoPaths {
		trimmed := strings.TrimSpace(repoPath)
		if trimmed == "" {
			continue
		}
		cfgPath := filepath.Join(trimmed, ".wb", "worktrees.yaml")
		cfg, ok, loadErr := loadBranchConfigFile(cfgPath)
		if loadErr != nil {
			return "", loadErr
		}
		if !ok || cfg.Umbrella.DefaultRegistry == nil {
			continue
		}
		value := *cfg.Umbrella.DefaultRegistry
		if repoRegistry != "" && repoRegistry != value {
			return "", fmt.Errorf("repositories disagree on umbrella.default_registry (%s sets %q, %s sets %q); pass an explicit <registry>:<id> reference",
				repoSource, repoRegistry, cfgPath, value)
		}
		repoRegistry = value
		repoSource = cfgPath
	}
	if repoRegistry != "" {
		return repoRegistry, nil
	}
	return registry, nil
}

// ResolveUmbrellaDefaultRegistryForSlugs resolves the default umbrella registry
// using fleet configuration and each repository slug's canonical checkout when
// present under projectsRoot.
func ResolveUmbrellaDefaultRegistryForSlugs(projectsRoot string, slugs []string) (string, error) {
	paths := make([]string, 0, len(slugs))
	for _, slug := range slugs {
		if canonical, err := CanonicalRepositoryPath(projectsRoot, slug); err == nil && canonical != "" {
			paths = append(paths, canonical)
		}
	}
	return ResolveUmbrellaDefaultRegistry(paths...)
}

// SetTaskUmbrella attaches a validated canonical umbrella reference to the
// effort(s) matching target by atomically writing worklogs/<effort>/umbrella.json
// under the effort's Work Log lock. Target may be a linked worktree path
// (including "."), a task name, or an effort ID.
func SetTaskUmbrella(ctx context.Context, projectsRoot, target string, ref umbrella.Ref) (SetUmbrellaResult, error) {
	return setTaskUmbrellaWithHooks(ctx, projectsRoot, target, ref, nil, nil)
}

func setTaskUmbrellaWithHooks(
	ctx context.Context,
	projectsRoot, target string,
	ref umbrella.Ref,
	afterLock func(),
	writeFile func(dir *os.File, name string, data []byte) error,
) (SetUmbrellaResult, error) {
	canonical, err := canonicalTypedUmbrellaRef(ref.String())
	if err != nil {
		return SetUmbrellaResult{}, err
	}
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return SetUmbrellaResult{}, err
	}
	targetName, err := resolveTaskForUmbrellaSet(ctx, home, target)
	if err != nil {
		return SetUmbrellaResult{}, err
	}
	if !validSafeSegment(targetName) {
		return SetUmbrellaResult{}, fmt.Errorf("invalid task name %q", targetName)
	}

	records, err := collectClaimsInHomeScoped(home, readDirNames, taskClaimScope(targetName))
	if err != nil {
		return SetUmbrellaResult{}, err
	}
	effortSet := map[string]bool{}
	repoSet := map[string]bool{}
	matchedClaims := 0
	displayTask := targetName
	for _, rec := range records {
		if rec.claim.Task == targetName || rec.claim.EffortID == targetName {
			if matchedClaims == 0 && rec.claim.Task != "" {
				displayTask = rec.claim.Task
			}
			matchedClaims++
			effortSet[rec.claim.EffortID] = true
			if rec.claim.Repository != "" {
				repoSet[rec.claim.Repository] = true
			}
		}
	}
	if matchedClaims == 0 {
		return SetUmbrellaResult{}, fmt.Errorf("no work-log claims found for task %q", targetName)
	}
	efforts := make([]string, 0, len(effortSet))
	for effort := range effortSet {
		efforts = append(efforts, effort)
	}
	sort.Strings(efforts)

	type heldEffort struct {
		effort string
		dir    *os.File
		unlock func()
	}
	held := make([]heldEffort, 0, len(efforts))
	defer func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i].unlock()
			_ = held[i].dir.Close()
		}
	}()
	for _, effort := range efforts {
		effortDir, _, unlock, lockErr := openLockedWorkLogEffort(home, effort)
		if lockErr != nil {
			return SetUmbrellaResult{}, fmt.Errorf("lock effort %s for umbrella update: %w", effort, lockErr)
		}
		held = append(held, heldEffort{effort: effort, dir: effortDir, unlock: unlock})
	}
	if afterLock != nil {
		afterLock()
	}

	if writeFile == nil {
		writeFile = func(dir *os.File, name string, data []byte) error {
			return filewrite.WriteBytesAtomicAt(dir, name, data, 0o600)
		}
	}
	doc := EffortUmbrella{
		Version: 1,
		Ref:     canonical,
		SetAt:   time.Now().UTC(),
		SetBy:   currentUmbrellaActor(),
	}
	encoded, _ := json.MarshalIndent(doc, "", "  ")
	encoded = append(encoded, '\n')
	for _, h := range held {
		if writeErr := writeFile(h.dir, effortUmbrellaFileName, encoded); writeErr != nil {
			return SetUmbrellaResult{}, fmt.Errorf("record effort umbrella for %s: %w", h.effort, writeErr)
		}
	}

	repos := make([]string, 0, len(repoSet))
	for repo := range repoSet {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	return SetUmbrellaResult{
		Task:         displayTask,
		Umbrella:     canonical,
		Claims:       matchedClaims,
		Repositories: repos,
	}, nil
}

func resolveTaskForUmbrellaSet(ctx context.Context, home, target string) (string, error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		trimmed = "."
	}
	if info, statErr := os.Stat(trimmed); statErr == nil && info.IsDir() {
		root, rootErr := RepositoryRootFor(ctx, trimmed)
		if rootErr == nil {
			if claim, _, _, claimErr := activeWorkLogClaimReadOnly(home, root); claimErr == nil && claim.EffortID != "" {
				return claim.EffortID, nil
			}
			if terminal, termErr := readWorkLogTerminalRecordReadOnly(home, root); termErr == nil && terminal != nil && terminal.EffortID != "" {
				return terminal.EffortID, nil
			}
			if manifest, manifestErr := ReadManifest(root); manifestErr == nil && manifest.EffortID != "" {
				return manifest.EffortID, nil
			}
		}
		return "", fmt.Errorf("directory %s is not a WB-managed worktree with a recorded task; pass a worktree path or task name", trimmed)
	}
	return trimmed, nil
}

// UmbrellaForWorktree returns the canonical umbrella reference bound to
// worktree's effort (worklogs/<effort>/umbrella.json), falling back to its
// claim or manifest only when the effort file does not yet exist.
func UmbrellaForWorktree(projectsRoot, worktree string) string {
	if home, err := wbhome.Root(projectsRoot); err == nil {
		if claim, _, _, claimErr := activeWorkLogClaimReadOnly(home, worktree); claimErr == nil {
			if ref := effectiveClaimUmbrella(home, claim); ref != "" {
				return ref
			}
		} else if terminal, termErr := readWorkLogTerminalRecordReadOnly(home, worktree); termErr == nil && terminal != nil {
			if ref := effectiveClaimUmbrella(home, terminal.Claim); ref != "" {
				return ref
			}
		}
	}
	if manifest, err := ReadManifest(worktree); err == nil {
		return strings.TrimSpace(manifest.Umbrella)
	}
	return ""
}

// UmbrellaForTask returns the canonical umbrella reference for task or effort,
// or "".
func UmbrellaForTask(projectsRoot, task string) string {
	task = strings.TrimSpace(task)
	if task == "" {
		return ""
	}
	records, err := collectAllClaims(projectsRoot)
	if err != nil {
		return ""
	}
	for _, rec := range records {
		if (rec.claim.Task == task || rec.claim.EffortID == task) && rec.umbrella != "" {
			return rec.umbrella
		}
	}
	return ""
}

// UmbrellaForPullRequest resolves the umbrella reference and task name for a
// pull request using explicit PR bindings, cleaned tasks, and (for unbound
// claims with a matching head repository) repository/branch claims.
func UmbrellaForPullRequest(projectsRoot, repository string, pullRequest int, headRepo, headRef string, cleanedTasks []string) (umbrella.Ref, string, bool) {
	records, err := collectAllClaims(projectsRoot)
	if err != nil {
		return umbrella.Ref{}, "", false
	}
	taskSet := make(map[string]bool, len(cleanedTasks))
	for _, t := range cleanedTasks {
		taskSet[t] = true
	}
	pick := func(rec claimRecord) (umbrella.Ref, string, bool) {
		if rec.umbrella == "" {
			return umbrella.Ref{}, "", false
		}
		ref, parseErr := umbrella.Parse(rec.umbrella, "")
		if parseErr != nil {
			return umbrella.Ref{}, "", false
		}
		return ref, rec.claim.Task, true
	}
	// 1. Exact PR binding match.
	for _, rec := range records {
		if rec.pr != nil && strings.EqualFold(rec.pr.Repository, repository) && rec.pr.PullRequest == pullRequest {
			if ref, task, ok := pick(rec); ok {
				return ref, task, true
			}
		}
	}
	// 2. Cleaned task match (never overriding a conflicting explicit PR binding).
	for _, rec := range records {
		if taskSet[rec.claim.Task] && strings.EqualFold(rec.claim.Repository, repository) &&
			(rec.pr == nil || rec.pr.PullRequest == pullRequest) {
			if ref, task, ok := pick(rec); ok {
				return ref, task, true
			}
		}
	}
	// 3. Repository + branch fallback only for unbound claims with matching head repository.
	if headRepo != "" && strings.EqualFold(headRepo, repository) && headRef != "" {
		for _, rec := range records {
			if rec.pr == nil && strings.EqualFold(rec.claim.Repository, repository) && rec.claim.Branch == headRef {
				if ref, task, ok := pick(rec); ok {
					return ref, task, true
				}
			}
		}
	}
	return umbrella.Ref{}, "", false
}

// UmbrellaMembers returns every recorded member (task, repository, branch, PR,
// and local head metadata) associated with ref across all WB homes under
// projectsRoot. Readiness to close is always determined separately from
// authoritative remote state, never from local receipts.
func UmbrellaMembers(projectsRoot string, ref umbrella.Ref) ([]umbrella.Member, error) {
	return umbrellaMembersWithContext(context.Background(), projectsRoot, ref)
}

func umbrellaMembersWithContext(ctx context.Context, projectsRoot string, ref umbrella.Ref) ([]umbrella.Member, error) {
	if ref.IsZero() {
		return nil, fmt.Errorf("umbrella reference is required")
	}
	target := ref.String()
	records, err := collectAllClaimsScoped(projectsRoot, umbrellaClaimScope(target))
	if err != nil {
		return nil, err
	}
	matched := make([]claimRecord, 0)
	for _, rec := range records {
		if strings.EqualFold(rec.umbrella, target) {
			matched = append(matched, rec)
		}
	}
	return buildMembersFromClaims(ctx, matched), nil
}

// TaskUmbrellaMembers returns the umbrella reference (if any) and every
// recorded member of task or effort.
func TaskUmbrellaMembers(projectsRoot, task string) (string, []umbrella.Member, error) {
	records, err := collectAllClaimsScoped(projectsRoot, taskClaimScope(task))
	if err != nil {
		return "", nil, err
	}
	matched := make([]claimRecord, 0)
	umbrellaRef := ""
	for _, rec := range records {
		if rec.claim.Task == task || rec.claim.EffortID == task {
			matched = append(matched, rec)
			if umbrellaRef == "" && rec.umbrella != "" {
				umbrellaRef = rec.umbrella
			}
		}
	}
	return umbrellaRef, buildMembersFromClaims(context.Background(), matched), nil
}

type claimCleanupRecord struct {
	effortID string
	runID    string
	record   workLogCleanupRecord
}

type claimRecord struct {
	home     string
	claim    workLogClaim
	umbrella string
	pr       *worktreeclaims.ClaimPullRequestBinding
	terminal *workLogTerminalRecord
	cleanup  *claimCleanupRecord
}

func canonicalTypedUmbrellaRef(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !umbrella.HasExplicitRegistry(trimmed) {
		return "", fmt.Errorf("umbrella reference %q must be a typed <registry>:<id> reference", raw)
	}
	ref, err := umbrella.Parse(trimmed, "")
	if err != nil {
		return "", err
	}
	return ref.String(), nil
}

func validateEffortUmbrella(doc EffortUmbrella) (string, error) {
	if doc.Version != 1 || doc.SetAt.IsZero() {
		return "", fmt.Errorf("invalid effort umbrella metadata")
	}
	return canonicalTypedUmbrellaRef(doc.Ref)
}

func readEffortUmbrellaAt(effortDir *os.File, effortPath string) (string, bool, error) {
	var doc EffortUmbrella
	if err := readJSONAt(effortDir, effortUmbrellaFileName, &doc); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read effort umbrella %s: %w", filepath.Join(effortPath, effortUmbrellaFileName), err)
	}
	canonical, err := validateEffortUmbrella(doc)
	if err != nil {
		return "", false, fmt.Errorf("validate effort umbrella %s: %w", filepath.Join(effortPath, effortUmbrellaFileName), err)
	}
	return canonical, true, nil
}

func effectiveEffortUmbrella(home, effortID, fallback string) (string, error) {
	if !validSafeSegment(effortID) {
		return strings.TrimSpace(fallback), nil
	}
	effortDir, effortPath, err := openWorkLogEffort(home, effortID, false)
	if errors.Is(err, os.ErrNotExist) {
		return strings.TrimSpace(fallback), nil
	}
	if err != nil {
		return "", fmt.Errorf("open work-log effort %s: %w", filepath.Join(home, "worklogs", effortID), err)
	}
	defer func() { _ = effortDir.Close() }()
	ref, found, err := readEffortUmbrellaAt(effortDir, effortPath)
	if err != nil {
		return "", err
	}
	if found {
		return ref, nil
	}
	return strings.TrimSpace(fallback), nil
}

func effectiveClaimUmbrella(home string, claim workLogClaim) string {
	ref, err := effectiveEffortUmbrella(home, claim.EffortID, claim.Umbrella)
	if err != nil {
		return ""
	}
	return ref
}

func openLockedWorkLogEffort(home, effortID string) (*os.File, string, func(), error) {
	effortDir, effortPath, err := openWorkLogEffort(home, effortID, false)
	if err != nil {
		return nil, "", nil, err
	}
	unlock, err := lockClaim(effortDir, "umbrella")
	if err != nil {
		_ = effortDir.Close()
		return nil, "", nil, err
	}
	return effortDir, effortPath, unlock, nil
}

func ensureEffortUmbrella(home, effortID, rawRef, setBy string, now time.Time) error {
	canonical, err := canonicalTypedUmbrellaRef(rawRef)
	if err != nil {
		return err
	}
	effortDir, effortPath, unlock, err := openLockedWorkLogEffort(home, effortID)
	if err != nil {
		return fmt.Errorf("lock effort %s for umbrella initialization: %w", effortID, err)
	}
	defer func() {
		unlock()
		_ = effortDir.Close()
	}()
	if _, found, readErr := readEffortUmbrellaAt(effortDir, effortPath); readErr != nil {
		return readErr
	} else if found {
		return nil
	}
	doc := EffortUmbrella{
		Version: 1,
		Ref:     canonical,
		SetAt:   now.UTC(),
		SetBy:   setBy,
	}
	encoded, _ := json.MarshalIndent(doc, "", "  ")
	encoded = append(encoded, '\n')
	return filewrite.WriteBytesAtomicAt(effortDir, effortUmbrellaFileName, encoded, 0o600)
}

func preserveLegacyEffortUmbrella(home string, claim workLogClaim, actor string) error {
	if _, err := effectiveEffortUmbrella(home, claim.EffortID, claim.Umbrella); err != nil {
		return err
	}
	if legacy := strings.TrimSpace(claim.Umbrella); legacy != "" {
		return ensureEffortUmbrella(home, claim.EffortID, legacy, actor, time.Now().UTC())
	}
	return nil
}

func currentUmbrellaActor() string {
	return currentUmbrellaActorFrom(RegisteredIdentity)
}

func currentUmbrellaActorFrom(resolve func() (AgentIdentity, bool)) string {
	if id, ok := resolve(); ok && strings.TrimSpace(id.AgentID) != "" {
		return strings.TrimSpace(id.AgentID)
	}
	return "wb"
}

func umbrellaCreatorActor(options WorkLogOptions) string {
	if actor := strings.TrimSpace(options.AgentID); actor != "" {
		return actor
	}
	if actor := strings.TrimSpace(options.Initiator); actor != "" {
		return actor
	}
	return currentUmbrellaActor()
}

func collectAllClaims(projectsRoot string) ([]claimRecord, error) {
	return collectAllClaimsScoped(projectsRoot, nil)
}

// claimScope narrows a Work Log scan to the efforts that can matter to one
// operation. candidate reports whether an effort could hold a wanted claim,
// given its umbrella.json (umb/hasUmb, or umbErr when it is unreadable) and
// the claims a light probe could read (probed is false when the probe could
// not read them all, which can never prove the effort unrelated). A nil scope
// scans strictly.
type claimScope struct {
	candidate func(effort, umb string, hasUmb bool, umbErr error, claims []workLogClaim, probed bool) bool
}

// umbrellaScanWarn reports a corrupt entry in an effort that cannot belong to
// the scanned umbrella or task. It is a variable so tests can capture it.
var umbrellaScanWarn = func(message string) { _, _ = fmt.Fprintln(os.Stderr, message) }

func readDirNames(dir *os.File) ([]string, error) { return dir.Readdirnames(-1) }

// taskClaimScope keeps efforts named target or holding a claim of task target.
func taskClaimScope(target string) *claimScope {
	return &claimScope{candidate: func(effort, _ string, _ bool, _ error, claims []workLogClaim, probed bool) bool {
		if effort == target || !probed {
			return true
		}
		for _, claim := range claims {
			if claim.Task == target {
				return true
			}
		}
		return false
	}}
}

// umbrellaClaimScope keeps efforts whose umbrella.json names ref, or, without
// one, whose claims carry ref. An unreadable umbrella.json cannot prove an
// effort unrelated, so it stays a candidate.
func umbrellaClaimScope(ref string) *claimScope {
	return &claimScope{candidate: func(_, umb string, hasUmb bool, umbErr error, claims []workLogClaim, probed bool) bool {
		if umbErr != nil {
			return true
		}
		if hasUmb {
			return strings.EqualFold(umb, ref)
		}
		if !probed {
			return true
		}
		for _, claim := range claims {
			if strings.EqualFold(strings.TrimSpace(claim.Umbrella), ref) {
				return true
			}
		}
		return false
	}}
}

// probeEffortClaims lightly reads every claim file of effort. It reports
// probed=false when any directory or claim cannot be read, because an effort
// whose claims cannot be read cannot be proven unrelated.
func probeEffortClaims(worklogs *os.File, effort string, readNames func(*os.File) ([]string, error)) ([]workLogClaim, bool) {
	effortDir, err := openPrivateChild(worklogs, effort, false)
	if err != nil {
		return nil, false
	}
	defer func() { _ = effortDir.Close() }()
	runsDir, err := openPrivateChild(effortDir, "runs", false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	defer func() { _ = runsDir.Close() }()
	runs, err := readNames(runsDir)
	if err != nil {
		return nil, false
	}
	var claims []workLogClaim
	for _, run := range runs {
		if !validSafeSegment(run) {
			return nil, false
		}
		runDir, runErr := openPrivateChild(runsDir, run, false)
		if runErr != nil {
			return nil, false
		}
		runClaims, ok := probeRunClaims(runDir, effort, run, readNames)
		_ = runDir.Close()
		if !ok {
			return nil, false
		}
		claims = append(claims, runClaims...)
	}
	return claims, true
}

func probeRunClaims(runDir *os.File, effort, run string, readNames func(*os.File) ([]string, error)) ([]workLogClaim, bool) {
	claimsDir, err := openPrivateChild(runDir, "claims", false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	defer func() { _ = claimsDir.Close() }()
	names, err := readNames(claimsDir)
	if err != nil {
		return nil, false
	}
	claimFiles := make(map[string]bool, len(names))
	for _, name := range names {
		claimFiles[name] = true
	}
	var claims []workLogClaim
	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue
		}
		if strings.HasSuffix(name, worktreeclaims.PullRequestBindingSuffix) {
			// An orphan or unsafe sidecar may hide a member whose claim is gone.
			if worktreeclaims.ValidatePullRequestBindingEntryShape(name, claimFiles) != nil {
				return nil, false
			}
			continue
		}
		claimID := strings.TrimSuffix(name, ".json")
		if name != claimID+".json" || !validClaimID(claimID) {
			return nil, false
		}
		var claim workLogClaim
		if readJSONAt(claimsDir, name, &claim) != nil || !claimIdentityValid(claim, claimID, effort, run) {
			return nil, false
		}
		claims = append(claims, claim)
	}
	return claims, true
}

// claimIdentityValid is the strict scan's corroboration of a claim against its
// file stem, effort and run, plus the fields every member must carry.
func claimIdentityValid(claim workLogClaim, claimID, effort, run string) bool {
	return claim.ClaimID == claimID && claim.EffortID == effort && claim.RunID == run &&
		strings.TrimSpace(claim.Task) != "" && strings.TrimSpace(claim.Repository) != ""
}

func collectAllClaimsScoped(projectsRoot string, scope *claimScope) ([]claimRecord, error) {
	resolution, err := wbhome.Resolve(projectsRoot)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var all []claimRecord
	for _, layout := range resolution.Read {
		home := filepath.Clean(layout.Home)
		if seen[home] {
			continue
		}
		seen[home] = true
		records, readErr := collectClaimsInHomeScoped(home, readDirNames, scope)
		if readErr != nil {
			return nil, readErr
		}
		all = append(all, records...)
	}
	return all, nil
}

func readSortedDirNames(dir *os.File, path string, readNames func(*os.File) ([]string, error)) ([]string, error) {
	names, err := readNames(dir)
	if err != nil {
		return nil, fmt.Errorf("read directory %s: %w", path, err)
	}
	sort.Strings(names)
	return names, nil
}

func collectClaimsInHome(home string) ([]claimRecord, error) {
	return collectClaimsInHomeWithReadNames(home, func(dir *os.File) ([]string, error) { return dir.Readdirnames(-1) })
}

func collectClaimsInHomeWithReadNames(home string, readNames func(*os.File) ([]string, error)) ([]claimRecord, error) {
	return collectClaimsInHomeScoped(home, readNames, nil)
}

// collectClaimsInHomeScoped scans home's efforts. With a scope, a failure
// inside an effort the scope proves unrelated is warned about and skipped;
// a failure inside a candidate effort still refuses, so close fails closed.
func collectClaimsInHomeScoped(home string, readNames func(*os.File) ([]string, error), scope *claimScope) ([]claimRecord, error) {
	worklogsPath := filepath.Join(home, "worklogs")
	worklogs, err := openAbsoluteDirectoryNoFollow(worklogsPath, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read worklogs directory %s: %w", worklogsPath, err)
	}
	defer func() { _ = worklogs.Close() }()
	efforts, err := readSortedDirNames(worklogs, worklogsPath, readNames)
	if err != nil {
		return nil, err
	}
	var records []claimRecord
	for _, effort := range efforts {
		effortPath := filepath.Join(worklogsPath, effort)
		if !validSafeSegment(effort) {
			return nil, fmt.Errorf("unsafe work-log effort entry %s", effortPath)
		}
		effortDir, openErr := openPrivateChild(worklogs, effort, false)
		if openErr != nil {
			return nil, fmt.Errorf("open work-log effort directory %s: %w", effortPath, openErr)
		}
		effortUmbrella, hasEffortUmbrella, umbErr := readEffortUmbrellaAt(effortDir, effortPath)
		var effortRecords []claimRecord
		var effortErr error
		if umbErr != nil {
			_ = effortDir.Close()
			effortErr = umbErr
		} else {
			effortRecords, effortErr = collectClaimsInEffort(home, effort, effortPath, effortDir, effortUmbrella, hasEffortUmbrella, readNames)
		}
		if effortErr != nil {
			if scope != nil {
				claims, ok := probeEffortClaims(worklogs, effort, readNames)
				if !scope.candidate(effort, effortUmbrella, hasEffortUmbrella, umbErr, claims, ok) {
					umbrellaScanWarn(fmt.Sprintf("warning: skipping unrelated work-log effort %s: %v", effort, effortErr))
					continue
				}
			}
			return nil, effortErr
		}
		records = append(records, effortRecords...)
	}
	return records, nil
}

// collectClaimsInEffort reads every run of one effort and closes effortDir.
func collectClaimsInEffort(home, effort, effortPath string, effortDir *os.File, effortUmbrella string, hasEffortUmbrella bool, readNames func(*os.File) ([]string, error)) ([]claimRecord, error) {
	var records []claimRecord
	runsPath := filepath.Join(effortPath, "runs")
	runsDir, runsErr := openPrivateChild(effortDir, "runs", false)
	_ = effortDir.Close()
	if errors.Is(runsErr, os.ErrNotExist) {
		return nil, nil
	}
	if runsErr != nil {
		return nil, fmt.Errorf("open work-log runs directory %s: %w", runsPath, runsErr)
	}
	defer func() { _ = runsDir.Close() }()
	runNames, readErr := readSortedDirNames(runsDir, runsPath, readNames)
	if readErr != nil {
		return nil, readErr
	}
	for _, run := range runNames {
		runPath := filepath.Join(runsPath, run)
		if !validSafeSegment(run) {
			return nil, fmt.Errorf("unsafe work-log run entry %s", runPath)
		}
		runDir, runOpenErr := openPrivateChild(runsDir, run, false)
		if runOpenErr != nil {
			return nil, fmt.Errorf("open work-log run directory %s: %w", runPath, runOpenErr)
		}
		runRecords, collectErr := collectClaimsInRun(home, effort, run, effortUmbrella, hasEffortUmbrella, runDir, runPath, readNames)
		_ = runDir.Close()
		if collectErr != nil {
			return nil, collectErr
		}
		records = append(records, runRecords...)
	}
	return records, nil
}

func collectClaimsInRun(home, effort, run, effortUmbrella string, hasEffortUmbrella bool, runDir *os.File, runPath string, readNames func(*os.File) ([]string, error)) ([]claimRecord, error) {
	claimsPath := filepath.Join(runPath, "claims")
	claimsDir, err := openPrivateChild(runDir, "claims", false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open work-log claims directory %s: %w", claimsPath, err)
	}
	defer func() { _ = claimsDir.Close() }()

	entries, err := readSortedDirNames(claimsDir, claimsPath, readNames)
	if err != nil {
		return nil, err
	}
	claimFiles := make(map[string]bool, len(entries))
	for _, name := range entries {
		claimFiles[name] = true
	}

	terminalsPath := filepath.Join(runPath, "terminals")
	terminalsDir, termDirErr := openPrivateChild(runDir, "terminals", false)
	if termDirErr != nil && !errors.Is(termDirErr, os.ErrNotExist) {
		return nil, fmt.Errorf("open work-log terminals directory %s: %w", terminalsPath, termDirErr)
	}
	if terminalsDir != nil {
		defer func() { _ = terminalsDir.Close() }()
	}

	cleanupsPath := filepath.Join(runPath, "cleanups")
	cleanupsDir, cleanDirErr := openPrivateChild(runDir, "cleanups", false)
	if cleanDirErr != nil && !errors.Is(cleanDirErr, os.ErrNotExist) {
		return nil, fmt.Errorf("open work-log cleanups directory %s: %w", cleanupsPath, cleanDirErr)
	}
	if cleanupsDir != nil {
		defer func() { _ = cleanupsDir.Close() }()
	}

	var records []claimRecord
	for _, name := range entries {
		if strings.HasPrefix(name, ".") {
			continue // incomplete atomic-write scratch
		}
		entryPath := filepath.Join(claimsPath, name)
		if strings.HasSuffix(name, worktreeclaims.PullRequestBindingSuffix) {
			if err := worktreeclaims.ValidatePullRequestBindingEntry(claimsDir, name, claimFiles, readJSONAt); err != nil {
				return nil, fmt.Errorf("validate pull request binding %s: %w", entryPath, err)
			}
			continue
		}
		claimID := strings.TrimSuffix(name, ".json")
		if name != claimID+".json" || !validClaimID(claimID) {
			return nil, fmt.Errorf("unsafe work-log claim entry %s", entryPath)
		}
		var claim workLogClaim
		if err := readJSONAt(claimsDir, name, &claim); err != nil {
			return nil, fmt.Errorf("read work-log claim %s: %w", entryPath, err)
		}
		if !claimIdentityValid(claim, claimID, effort, run) {
			return nil, fmt.Errorf("corroborate work-log claim identity %s: mismatched claim_id, effort_id, run_id, task, or repository", entryPath)
		}

		umbrellaRef := effortUmbrella
		if !hasEffortUmbrella {
			umbrellaRef = strings.TrimSpace(claim.Umbrella)
		}
		rec := claimRecord{
			home:     home,
			claim:    claim,
			umbrella: umbrellaRef,
		}

		if pr, found, err := worktreeclaims.ReadValidatedPullRequestBinding(claimsDir, claim, readJSONAt); err != nil {
			return nil, fmt.Errorf("validate pull request binding %s: %w", filepath.Join(claimsPath, claimID+worktreeclaims.PullRequestBindingSuffix), err)
		} else if found {
			rec.pr = &pr
		}

		if terminalsDir != nil {
			termPath := filepath.Join(terminalsPath, claimID+".json")
			var term workLogTerminalRecord
			if termErr := readJSONAt(terminalsDir, claimID+".json", &term); termErr == nil {
				if err := corroborateTerminalForClaim(claim, term); err != nil {
					return nil, fmt.Errorf("validate work-log terminal %s: %w", termPath, err)
				}
				rec.terminal = &term
			} else if !errors.Is(termErr, os.ErrNotExist) {
				return nil, fmt.Errorf("read work-log terminal %s: %w", termPath, termErr)
			}
		}

		if cleanupsDir != nil {
			cleanPath := filepath.Join(cleanupsPath, claimID+".json")
			var clean workLogCleanupRecord
			if cleanErr := readJSONAt(cleanupsDir, claimID+".json", &clean); cleanErr == nil {
				if err := corroborateCleanupForClaim(claim, rec.terminal, clean); err != nil {
					return nil, fmt.Errorf("validate work-log cleanup %s: %w", cleanPath, err)
				}
				rec.cleanup = &claimCleanupRecord{
					effortID: effort,
					runID:    run,
					record:   clean,
				}
			} else if !errors.Is(cleanErr, os.ErrNotExist) {
				return nil, fmt.Errorf("read work-log cleanup %s: %w", cleanPath, cleanErr)
			}
		}

		records = append(records, rec)
	}
	return records, nil
}

func corroborateTerminalForClaim(claim workLogClaim, term workLogTerminalRecord) error {
	if term.ClaimID != claim.ClaimID ||
		term.EffortID != claim.EffortID ||
		term.RunID != claim.RunID ||
		term.Task != claim.Task ||
		term.Repository != claim.Repository ||
		term.Branch != claim.Branch ||
		filepath.Clean(term.Worktree) != filepath.Clean(claim.Worktree) ||
		term.Lifecycle != "terminal" ||
		term.SealedAt.IsZero() {
		return fmt.Errorf("terminal identity does not match claim %s", claim.ClaimID)
	}
	return nil
}

func corroborateCleanupForClaim(claim workLogClaim, term *workLogTerminalRecord, clean workLogCleanupRecord) error {
	if clean.ClaimID != claim.ClaimID || !worktreeproof.IsGitObjectID(clean.FinalCommit) || clean.CleanedAt.IsZero() {
		return fmt.Errorf("cleanup identity does not match claim %s", claim.ClaimID)
	}
	if term != nil && clean.TerminalFinalCommit != "" && clean.TerminalFinalCommit != term.FinalCommit {
		return fmt.Errorf("cleanup terminal_final_commit %q does not match terminal %q for claim %s", clean.TerminalFinalCommit, term.FinalCommit, claim.ClaimID)
	}
	return nil
}

type claimIdentityKey struct {
	home     string
	effortID string
	runID    string
	claimID  string
}

func claimKeyFor(rec claimRecord) claimIdentityKey {
	return claimIdentityKey{
		home:     rec.home,
		effortID: rec.claim.EffortID,
		runID:    rec.claim.RunID,
		claimID:  rec.claim.ClaimID,
	}
}

func buildMembersFromClaims(ctx context.Context, records []claimRecord) []umbrella.Member {
	if len(records) == 0 {
		return nil
	}
	// Scope claim identity and handoff supersession by (home, effort, run, claimID)
	// so historical handoffs in earlier runs can never hide active claims in later runs.
	byKey := make(map[claimIdentityKey]claimRecord, len(records))
	for _, rec := range records {
		byKey[claimKeyFor(rec)] = rec
	}
	superseded := map[claimIdentityKey]bool{}
	for _, rec := range records {
		if rec.terminal != nil && rec.terminal.SuccessorClaimID != "" {
			succKey := claimIdentityKey{
				home:     rec.home,
				effortID: rec.claim.EffortID,
				runID:    rec.claim.RunID,
				claimID:  rec.terminal.SuccessorClaimID,
			}
			if _, hasSuccessor := byKey[succKey]; hasSuccessor {
				superseded[claimKeyFor(rec)] = true
			}
		}
	}

	// Deduplicate by (task, repository), preferring active (non-terminal) claims
	// over historical terminal claims, then latest RecordedAt.
	type memberKey struct{ task, repo string }
	selected := make(map[memberKey]claimRecord, len(records))
	for _, rec := range records {
		if superseded[claimKeyFor(rec)] {
			continue
		}
		key := memberKey{task: rec.claim.Task, repo: rec.claim.Repository}
		prev, exists := selected[key]
		if !exists || claimRecordSupersedesMember(rec, prev) {
			selected[key] = rec
		}
	}

	members := make([]umbrella.Member, 0, len(selected))
	for _, rec := range selected {
		members = append(members, memberFromClaim(ctx, rec))
	}
	sort.Slice(members, func(i, j int) bool {
		if members[i].Task != members[j].Task {
			return members[i].Task < members[j].Task
		}
		return members[i].Repository < members[j].Repository
	})
	return members
}

func claimRecordSupersedesMember(candidate, current claimRecord) bool {
	candActive := candidate.terminal == nil
	currActive := current.terminal == nil
	if candActive != currActive {
		return candActive
	}
	if !candidate.claim.RecordedAt.Equal(current.claim.RecordedAt) {
		return candidate.claim.RecordedAt.After(current.claim.RecordedAt)
	}
	if candidate.claim.RunID != current.claim.RunID {
		return candidate.claim.RunID > current.claim.RunID
	}
	return candidate.claim.ClaimID > current.claim.ClaimID
}

// resolveClaimRelocation resolves a claim's current checkout location through
// its relocation-receipt journal; a seam so tests can inject resolution
// failures without forging a journal.
var resolveClaimRelocation = resolveSettledRelocationChain

// resolveCompletedRelocationChain walks the completed relocation receipts; a
// seam so tests can fail it after the pending-intent check passes.
var resolveCompletedRelocationChain = resolveRelocationChain

// settledRelocation is a claim's resolved location plus the identity of the
// relocation journal it was resolved from (every intent and completion
// operation ID), so two resolutions can be compared for an intervening move
// even when it was reversed back to the same path.
type settledRelocation struct {
	workLogRelocationResolution
	journalKey string
}

// resolveSettledRelocationChain resolves the claim's completed relocation
// chain, refusing while any relocation intent has no completion receipt: an
// interrupted move may already have placed the checkout (and work newer than
// its terminal record) at a destination the completed chain does not name.
func resolveSettledRelocationChain(home string, claim workLogClaim) (settledRelocation, error) {
	run, runPath, err := openWorkLogRun(home, claim.EffortID, claim.RunID, false)
	if err != nil {
		return settledRelocation{}, err
	}
	journal, err := openRelocationJournal(run, runPath, claim)
	_ = run.Close()
	if err != nil {
		return settledRelocation{}, err
	}
	pending := make([]string, 0, len(journal.intents))
	operations := make([]string, 0, len(journal.intents))
	for operationID := range journal.intents {
		operations = append(operations, operationID)
		if _, completed := journal.receipts[operationID]; !completed {
			pending = append(pending, operationID)
		}
	}
	if len(pending) > 0 {
		sort.Strings(pending)
		return settledRelocation{}, fmt.Errorf("relocation %s is pending (interrupted move); finish or recover it before closing", strings.Join(pending, ", "))
	}
	resolved, err := resolveCompletedRelocationChain(home, claim)
	if err != nil {
		return settledRelocation{}, err
	}
	// Every completion is bound to an intent (openRelocationJournal), so the
	// sorted operation IDs identify the whole settled journal.
	sort.Strings(operations)
	return settledRelocation{workLogRelocationResolution: resolved, journalKey: strings.Join(operations, ",")}, nil
}

func memberFromClaim(ctx context.Context, rec claimRecord) umbrella.Member {
	member := umbrella.Member{
		Task:       rec.claim.Task,
		Repository: rec.claim.Repository,
		Branch:     rec.claim.Branch,
		ClaimID:    rec.claim.ClaimID,
		BaseSHA:    rec.claim.BaseSHA,
		RecordedAt: rec.claim.RecordedAt,
		State:      "active",
	}
	if rec.pr != nil {
		member.PullRequest = rec.pr.PullRequest
		member.PullRequestURL = rec.pr.URL
	}
	if rec.terminal != nil && rec.terminal.Disposition != "" {
		member.State = rec.terminal.Disposition
	}

	// 0. claim.Worktree is immutable; `wb worktree relocate` and repository
	//    relocations record later moves separately. Resolve the corroborated
	//    relocation chain first so a moved checkout is never mistaken for a
	//    removed one (which would fall back to a stale terminal head).
	worktree := strings.TrimSpace(rec.claim.Worktree)
	journalKey := ""
	if worktree != "" {
		resolved, err := resolveClaimRelocation(rec.home, rec.claim)
		if err != nil {
			member.BlockingReason = fmt.Sprintf("unverifiable checkout location: relocation chain: %v", err)
			return member
		}
		worktree = resolved.worktree
		member.Repository = resolved.repository
		journalKey = resolved.journalKey
	}

	// 1. Checkout still exists at the claim's current (relocation-resolved)
	//    worktree path: require full read-only identity corroboration and use
	//    the checkout's live HEAD (covering continued work after finalize).
	if worktree != "" {
		_, statErr := os.Stat(worktree)
		if statErr == nil {
			proj, projErr := readWorkLogProjectionForReadOnlyClaim(worktree)
			if projErr != nil {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout projection: %v", projErr)
				return member
			}
			if proj.EffortID != rec.claim.EffortID {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout identity: effort_id mismatch (checkout %q, claim %q)", proj.EffortID, rec.claim.EffortID)
				return member
			}
			if proj.RunID != rec.claim.RunID {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout identity: run_id mismatch (checkout %q, claim %q)", proj.RunID, rec.claim.RunID)
				return member
			}
			if proj.ClaimID != rec.claim.ClaimID {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout identity: claim_id mismatch (checkout %q, claim %q)", proj.ClaimID, rec.claim.ClaimID)
				return member
			}
			if _, gitMetaErr := os.Stat(filepath.Join(worktree, ".git")); gitMetaErr != nil {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout git metadata: %v", gitMetaErr)
				return member
			}
			liveBranch, branchErr := git(ctx, worktree, "symbolic-ref", "--quiet", "--short", "HEAD")
			if branchErr != nil {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout identity: branch lookup failed: %v", branchErr)
				return member
			}
			if liveBranch == "" || liveBranch != rec.claim.Branch {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout identity: branch mismatch (checkout %q, claim %q)", liveBranch, rec.claim.Branch)
				return member
			}
			head, headErr := git(ctx, worktree, "rev-parse", "HEAD")
			if headErr != nil {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout head: %v", headErr)
				return member
			}
			if !worktreeproof.IsGitObjectID(head) {
				member.BlockingReason = fmt.Sprintf("unverifiable checkout head: invalid commit %q", head)
				return member
			}
			member.HeadSHA = head
			return member
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			member.BlockingReason = fmt.Sprintf("unverifiable checkout path: %v", statErr)
			return member
		}
	}

	// 2. Checkout no longer exists. Re-read the relocation journal before
	//    trusting recorded evidence: relocation writes its intent before it
	//    moves the checkout, so a move that began after the first read and
	//    made the checkout disappear is visible now (as a pending intent or a
	//    changed location) and must refuse rather than fall back to a stale
	//    terminal head.
	if worktree != "" {
		again, err := resolveClaimRelocation(rec.home, rec.claim)
		if err != nil {
			member.BlockingReason = fmt.Sprintf("unverifiable checkout location: relocation chain: %v", err)
			return member
		}
		if again.worktree != worktree || again.repository != member.Repository || again.journalKey != journalKey {
			member.BlockingReason = fmt.Sprintf("unverifiable checkout location: relocated during inspection (now %s); retry", again.worktree)
			return member
		}
	}
	//    Then prefer a corroborated cleanup record over the terminal record,
	//    and never fall back to any uncorroborated SHA.
	if rec.cleanup != nil {
		if rec.cleanup.effortID != rec.claim.EffortID {
			member.BlockingReason = fmt.Sprintf("unverifiable cleanup record: effort_id mismatch (cleanup %q, claim %q)", rec.cleanup.effortID, rec.claim.EffortID)
			return member
		}
		if rec.cleanup.runID != rec.claim.RunID {
			member.BlockingReason = fmt.Sprintf("unverifiable cleanup record: run_id mismatch (cleanup %q, claim %q)", rec.cleanup.runID, rec.claim.RunID)
			return member
		}
		if err := corroborateCleanupForClaim(rec.claim, rec.terminal, rec.cleanup.record); err != nil {
			member.BlockingReason = fmt.Sprintf("unverifiable cleanup record: %v", err)
			return member
		}
		member.HeadSHA = rec.cleanup.record.FinalCommit
		return member
	}
	if rec.terminal != nil {
		if worktreeproof.IsGitObjectID(rec.terminal.FinalCommit) {
			member.HeadSHA = rec.terminal.FinalCommit
			return member
		}
		member.BlockingReason = fmt.Sprintf("unverifiable terminal record: invalid final_commit %q", rec.terminal.FinalCommit)
		return member
	}
	member.BlockingReason = "unverifiable member: checkout missing and no cleanup or terminal final_commit recorded"
	return member
}
