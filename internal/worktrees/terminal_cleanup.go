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

// FindTerminalCleanupProof searches WB's recognized private report layouts for
// a successful terminal cleanup of one exact managed-worktree identity.
// Absence is never evidence: only a structurally valid applied cleanup receipt
// with the expected repository, target, task, path, and branch is accepted.
//
// Two layouts hold such receipts. `wb worktree retire` and `wb clean` write
// reports/worktree-cleanup/<at>/cleanup.json. `wb worktree gc` retires each
// checkout through the same cleanup transaction, but files that transaction's
// receipt at reports/worktree-gc/<sweep>/<task>/<owner-repo>/cleanup.json so
// that two checkouts retired in one sweep cannot overwrite each other. A
// checkout retired by gc is exactly as retired as one retired by cleanup, so
// both layouts are proof, and the latest receipt across both decides.
func FindTerminalCleanupProof(projectsRoot, repository, target, task, worktree, branch string) (*TerminalCleanupProof, error) {
	return findTerminalCleanupProofWithReadDir(projectsRoot, repository, target, task, worktree, branch, os.ReadDir)
}

// terminalCleanupScan accumulates every exact match and the latest receipt
// whose content cannot be trusted, across every layout and WB home searched.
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
		repository: repository, target: target, task: task, worktree: worktree, branch: branch,
		canonical: canonical, readDir: readDir,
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
	sort.Slice(scan.matches, func(i, j int) bool { return scan.matches[i].GeneratedAt.Before(scan.matches[j].GeneratedAt) })
	proof := scan.matches[len(scan.matches)-1]
	if !scan.latestUnverifiable.Before(proof.GeneratedAt) {
		return nil, fmt.Errorf("later cleanup receipt %s is unverifiable; cannot establish latest terminal cleanup for %s", scan.latestUnverifiablePath, worktree)
	}
	if !proof.Result.Eligible || !proof.Result.Applied || !proof.Result.Clean || !proof.Result.IntegratedAtOrigin ||
		!proof.Result.WorktreeGone || !proof.Result.BranchDeleted || proof.Result.RemoteTargetSHA == "" {
		return nil, fmt.Errorf("latest cleanup receipt %s does not prove retired replacement %s completed", proof.ReportPath, worktree)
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
// cleanup.json. The sweep directory names when the sweep started, not when
// this checkout's cleanup ran, so it bounds the receipt's generated_at only
// from below. The task and repository directories bind the path to the exact
// identity; the receipt's own task and result must still match it.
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
		taskDir := filepath.Join(sweep, s.task)
		dir := filepath.Join(taskDir, repositorySegment)
		path := filepath.Join(dir, "cleanup.json")
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			s.unverifiable(latestModTime(sweptAt, sweep), path)
			continue
		}
		present, trusted := realDirectory(taskDir)
		if present && trusted {
			present, trusted = realDirectory(dir)
		}
		if !present {
			// This sweep never retired this task in this repository.
			continue
		}
		if !trusted {
			s.unverifiable(latestModTime(sweptAt, taskDir, dir), path)
			continue
		}
		report, readErr := readCleanupReportFile(path)
		if readErr != nil || report.GeneratedAt.Before(sweptAt) {
			// The sweep time is only a lower bound for when this checkout's
			// receipt was written or abandoned, so an untrustworthy receipt
			// is dated by the latest filesystem evidence of it instead.
			s.unverifiable(latestModTime(sweptAt, dir, path), path)
			continue
		}
		s.consider(path, report)
	}
	return nil
}

// consider records a structurally valid receipt when it selects exactly the
// expected task and holds exactly one result for the exact identity.
func (s *terminalCleanupScan) consider(path string, report cleanupReport) {
	if report.Phase != "applied" || !report.Apply || !cleanupReportSelectsTask(report, s.task) {
		return
	}
	var matched []CleanupResult
	for _, result := range report.Results {
		if result.Repository == s.repository && result.Task == s.task && filepath.Clean(result.WorktreeDir) == filepath.Clean(s.worktree) && result.Branch == s.branch {
			matched = append(matched, result)
		}
	}
	if len(matched) != 1 {
		return
	}
	result := matched[0]
	if result.Base != s.target || result.HeadSHA == "" || filepath.Clean(result.CanonicalDir) != filepath.Clean(s.canonical) {
		return
	}
	s.matches = append(s.matches, TerminalCleanupProof{ReportPath: path, ReportSHA256: report.fileSHA256, GeneratedAt: report.GeneratedAt, Result: result})
}

// realDirectory reports whether path exists and, if so, whether it is a real
// directory rather than a file, a symlink, or something unreadable.
func realDirectory(path string) (present, trusted bool) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, false
	}
	return true, err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

// latestModTime returns the latest of a lower bound and the modification
// times of the paths that exist.
func latestModTime(lowerBound time.Time, paths ...string) time.Time {
	latest := lowerBound
	for _, path := range paths {
		if info, err := os.Lstat(path); err == nil && info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest
}

func cleanupReportSelectsTask(report cleanupReport, task string) bool {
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
