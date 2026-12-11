package worktrees

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/wbhome"
)

// readCleanupReportFile is the shared trust boundary for cleanup receipts.
// Both chronological validation and retired-worktree lookup must interpret
// the same complete, regular JSON file before judging its identity or outcome.
func readCleanupReportFile(path string) (cleanupReport, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return cleanupReport{}, fmt.Errorf("stat terminal cleanup report %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return cleanupReport{}, fmt.Errorf("terminal cleanup report %s is not a regular file", path)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return cleanupReport{}, fmt.Errorf("read terminal cleanup report %s: %w", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	var report cleanupReport
	if err := decoder.Decode(&report); err != nil {
		return cleanupReport{}, fmt.Errorf("decode terminal cleanup report %s: %w", path, err)
	}
	if err := requireJSONEOF(decoder); err != nil {
		return cleanupReport{}, fmt.Errorf("decode terminal cleanup report %s: %w", path, err)
	}
	report.fileSHA256 = fmt.Sprintf("%x", sha256.Sum256(contents))
	return report, nil
}

// TerminalCleanupProof is the exact successful cleanup result for one retired
// managed worktree. Callers must still revalidate its Git ancestry against the
// current remote target; this proves only the local identity and terminal WB
// lifecycle transition recorded before the checkout disappeared.
type TerminalCleanupProof struct {
	ReportPath   string
	ReportSHA256 string
	GeneratedAt  time.Time
	Result       CleanupResult
}

// cleanupReportTimestampLayout names both a cleanup apply directory and a gc
// sweep directory.
const cleanupReportTimestampLayout = "20060102T150405.000000000Z"

// fileSystemTimeSlack pads a modification time used to date an untrustworthy
// receipt. Filesystem timestamps can be coarser than, or lag, the wall clock
// that stamps generated_at, so an abandoned receipt written just after a
// success must not appear to precede it.
const fileSystemTimeSlack = time.Second

// FindTerminalCleanupProof searches WB's recognized private report layouts for
// a successful terminal cleanup of one exact managed-worktree identity.
// Absence is never evidence: only a structurally valid applied cleanup receipt
// with the expected repository, target, task, path, and branch is accepted.
//
// Two layouts hold such receipts, both written by the one cleanup transaction.
// `wb worktree retire` writes reports/worktree-cleanup/<at>/cleanup.json; a
// historical fleet --all-merged sweep wrote the same file naming no task, and
// is bound to this identity by its exact result row alone.
// `wb worktree gc`, and `wb clean` through it, files each retired checkout's
// receipt at reports/worktree-gc/<sweep>/<task>/<owner-repo>/cleanup.json so
// that two checkouts retired in one sweep cannot overwrite each other. Both
// layouts are proof, and the latest receipt across both decides.
func FindTerminalCleanupProof(projectsRoot, repository, target, task, worktree, branch string) (*TerminalCleanupProof, error) {
	return findTerminalCleanupProofWithReadDir(projectsRoot, repository, target, task, worktree, branch, os.ReadDir)
}

// terminalCleanupScan accumulates every exact match and the latest receipt
// whose content cannot be trusted, across every layout and WB home searched.
// worktree and canonical are held already cleaned.
type terminalCleanupScan struct {
	repository, target, task, worktree, branch, canonical string

	readDir                func(string) ([]os.DirEntry, error)
	matches                []TerminalCleanupProof
	latestUnverifiable     time.Time
	latestUnverifiablePath string
}

func findTerminalCleanupProofWithReadDir(projectsRoot, repository, target, task, worktree, branch string, readDir func(string) ([]os.DirEntry, error)) (*TerminalCleanupProof, error) {
	if _, _, err := splitRepository(repository); err != nil {
		return nil, fmt.Errorf("invalid terminal cleanup repository: %w", err)
	}
	if !validSafeSegment(task) || !filepath.IsAbs(worktree) || branch == "" || target == "" {
		return nil, errors.New("terminal cleanup lookup identity is incomplete")
	}
	canonical, err := CanonicalRepositoryPath(projectsRoot, repository)
	if err != nil {
		return nil, err
	}
	resolution, err := wbhome.Resolve(projectsRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve WB home for terminal cleanup lookup: %w", err)
	}

	scan := &terminalCleanupScan{
		repository: repository, target: target, task: task, worktree: filepath.Clean(worktree), branch: branch,
		canonical: filepath.Clean(canonical), readDir: readDir,
	}
	for _, layout := range resolution.Read {
		if err := scan.scanCleanupReports(filepath.Join(layout.Home, "reports", "worktree-cleanup")); err != nil {
			return nil, err
		}
		if err := scan.scanGCSweepReports(filepath.Join(layout.Home, "reports", "worktree-gc")); err != nil {
			return nil, err
		}
	}
	if len(scan.matches) == 0 {
		return nil, fmt.Errorf("no terminal cleanup receipt proves retired replacement %s", worktree)
	}
	sort.SliceStable(scan.matches, func(i, j int) bool { return scan.matches[i].GeneratedAt.Before(scan.matches[j].GeneratedAt) })
	proof := scan.matches[len(scan.matches)-1]
	if !scan.latestUnverifiable.Before(proof.GeneratedAt) {
		return nil, fmt.Errorf("later cleanup receipt %s is unverifiable; cannot establish latest terminal cleanup for %s", scan.latestUnverifiablePath, worktree)
	}
	// Receipts from different layouts or homes can share one generated_at.
	// Nothing orders them, so every receipt at the latest instant must prove
	// the retirement completed.
	for index := len(scan.matches) - 1; index >= 0 && scan.matches[index].GeneratedAt.Equal(proof.GeneratedAt); index-- {
		latest := scan.matches[index]
		if !latest.Result.Eligible || !latest.Result.Applied || !latest.Result.Clean || !latest.Result.IntegratedAtOrigin ||
			!latest.Result.WorktreeGone || !latest.Result.BranchDeleted || latest.Result.RemoteTargetSHA == "" {
			return nil, fmt.Errorf("latest cleanup receipt %s does not prove retired replacement %s completed", latest.ReportPath, worktree)
		}
	}
	return &proof, nil
}

// readReportRoot lists one report layout root. A missing root holds nothing;
// a root that is not a real directory cannot be trusted at all.
func (s *terminalCleanupScan) readReportRoot(reportsRoot string) ([]os.DirEntry, error) {
	rootInfo, statErr := os.Lstat(reportsRoot)
	if errors.Is(statErr, os.ErrNotExist) {
		return nil, nil
	}
	if statErr != nil {
		return nil, fmt.Errorf("inspect terminal cleanup report root %s: %w", reportsRoot, statErr)
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("terminal cleanup report root %s is not a real directory", reportsRoot)
	}
	entries, readErr := s.readDir(reportsRoot)
	if readErr != nil {
		return nil, fmt.Errorf("read terminal cleanup report root %s: %w", reportsRoot, readErr)
	}
	return entries, nil
}

func (s *terminalCleanupScan) unverifiable(at time.Time, path string) {
	if at.After(s.latestUnverifiable) {
		s.latestUnverifiable, s.latestUnverifiablePath = at, path
	}
}

// scanCleanupReports reads reports/worktree-cleanup/<at>/cleanup.json, where
// the directory name is the receipt's exact generated_at.
func (s *terminalCleanupScan) scanCleanupReports(reportsRoot string) error {
	entries, err := s.readReportRoot(reportsRoot)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		recordedAt, parseErr := time.Parse(cleanupReportTimestampLayout, entry.Name())
		if parseErr != nil {
			continue
		}
		path := filepath.Join(reportsRoot, entry.Name(), "cleanup.json")
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			s.unverifiable(recordedAt, path)
			continue
		}
		report, readErr := readCleanupReportFile(path)
		if readErr != nil || !report.GeneratedAt.Equal(recordedAt) {
			// A later unreadable or malformed report could be a failed
			// retry for this task. Its identity cannot be trusted, even if
			// it belongs to another task, so an older success cannot prove
			// the latest cleanup completed.
			s.unverifiable(recordedAt, path)
			continue
		}
		s.consider(path, report)
	}
	return nil
}

// scanGCSweepReports reads reports/worktree-gc/<sweep>/<task>/<owner-repo>/
// cleanup.json. The task and repository directories bind the path to the
// exact identity; the receipt's own task and result must still match it.
//
// WB creates every level as a real directory and the receipt as a regular
// file, so anything else at this identity's path, or a level that cannot be
// inspected, refuses the lookup outright. The sweep directory names when the
// sweep started, not when this checkout's cleanup ran, so it only bounds the
// receipt's generated_at from below. A missing or unreadable receipt is
// therefore dated by its own filesystem evidence, never by the sweep alone.
func (s *terminalCleanupScan) scanGCSweepReports(reportsRoot string) error {
	entries, err := s.readReportRoot(reportsRoot)
	if err != nil {
		return err
	}
	repositorySegment := strings.ReplaceAll(s.repository, "/", "-")
	for _, entry := range entries {
		sweptAt, parseErr := time.Parse(cleanupReportTimestampLayout, entry.Name())
		if parseErr != nil {
			continue
		}
		sweep := filepath.Join(reportsRoot, entry.Name())
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("terminal cleanup gc sweep %s is not a real directory", sweep)
		}
		dir := filepath.Join(sweep, s.task, repositorySegment)
		dirInfo, present, err := inspectGCReportDirectories(filepath.Join(sweep, s.task), dir)
		if err != nil {
			return err
		}
		if !present {
			// This sweep never retired this task in this repository.
			continue
		}
		path := filepath.Join(dir, "cleanup.json")
		fileInfo, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			// The sweep began this checkout's cleanup and never recorded it.
			s.unverifiable(fileSystemTime(sweptAt, dirInfo), path)
			continue
		}
		if statErr != nil || !fileInfo.Mode().IsRegular() {
			return fmt.Errorf("terminal cleanup gc receipt %s is not an inspectable regular file", path)
		}
		report, readErr := readCleanupReportFile(path)
		if readErr != nil || report.GeneratedAt.Before(sweptAt) {
			s.unverifiable(fileSystemTime(sweptAt, dirInfo, fileInfo), path)
			continue
		}
		s.consider(path, report)
	}
	return nil
}

// consider records a structurally valid receipt when it selects exactly the
// expected task and holds exactly one result for the exact identity. A
// receipt holding several results for that identity is ambiguous and is
// recorded as unverifiable at its own instant.
func (s *terminalCleanupScan) consider(path string, report cleanupReport) {
	if report.Phase != "applied" || !report.Apply || !cleanupReportSelectsTask(report, s.task) {
		return
	}
	var matched []CleanupResult
	for _, result := range report.Results {
		if result.Repository == s.repository && result.Task == s.task && filepath.Clean(result.WorktreeDir) == s.worktree && result.Branch == s.branch {
			matched = append(matched, result)
		}
	}
	if len(matched) == 0 {
		return
	}
	if len(matched) > 1 {
		// Two rows for one exact identity contradict each other, and a sweep
		// lists every candidate it saw. Neither row can be trusted, so the
		// receipt casts doubt on any earlier proof instead of being skipped.
		s.unverifiable(report.GeneratedAt, path)
		return
	}
	result := matched[0]
	if result.Base != s.target || result.HeadSHA == "" || filepath.Clean(result.CanonicalDir) != s.canonical {
		return
	}
	s.matches = append(s.matches, TerminalCleanupProof{ReportPath: path, ReportSHA256: report.fileSHA256, GeneratedAt: report.GeneratedAt, Result: result})
}

// inspectGCReportDirectories walks nested directories outermost first, so no
// level is ever reached through a symlink. It returns the innermost level's
// information, or present=false as soon as one level does not exist.
func inspectGCReportDirectories(levels ...string) (os.FileInfo, bool, error) {
	var info os.FileInfo
	for _, level := range levels {
		var err error
		info, err = os.Lstat(level)
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("terminal cleanup gc report directory %s is not an inspectable real directory", level)
		}
	}
	return info, true, nil
}

// fileSystemTime returns the latest of a lower bound and each modification
// time padded by fileSystemTimeSlack.
func fileSystemTime(lowerBound time.Time, infos ...os.FileInfo) time.Time {
	latest := lowerBound
	for _, info := range infos {
		if at := info.ModTime().Add(fileSystemTimeSlack); at.After(latest) {
			latest = at
		}
	}
	return latest
}

// cleanupReportSelectsTask reports whether a receipt is about this task, so
// its result rows can prove, or cast doubt on, the task's retirement.
//
// A named retirement records the task it selected. A fleet sweep
// (`wb worktree cleanup --all-merged`, until `wb clean` replaced it on
// 2026-10-30) selected every task and named none: the writer left task and
// tasks empty, and such receipts remain the only record of what it retired.
// For such a sweep only the result rows bind it to an identity, and consider
// still demands exactly one row for the exact repository, task, worktree,
// branch, target and canonical path. A task-less receipt that is not a sweep remains unattributable.
func cleanupReportSelectsTask(report cleanupReport, task string) bool {
	if report.AllMerged {
		// The writer refused to combine --all-merged with named tasks, so a
		// sweep that also names one is malformed and selects nothing.
		return report.Task == "" && len(report.Tasks) == 0
	}
	selected := 0
	if report.Task == task {
		selected++
	}
	for _, candidate := range report.Tasks {
		if candidate == task {
			selected++
		}
	}
	return selected == 1
}
